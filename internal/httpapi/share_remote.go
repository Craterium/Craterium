package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/federation"
	"github.com/Craterium/Craterium/internal/notifier"
	"github.com/Craterium/Craterium/internal/store"
)

// Shared servers, the side that shows a server another panel runs
// (docs/decisions.md, "Shared servers"). An admin pastes a share code; this
// panel claims it from the owner panel and keeps the credential. The server
// then has a local id: /api/v1/servers/{local id}/... is checked here
// (local grants, admins see all) and passed on to the owner, which checks
// it again against the share. The owner is polled in the background for the
// server list, with backoff while it cannot be reached.

const (
	remotePollEvery   = 30 * time.Second
	remoteBackoffMax  = 15 * time.Minute
	remoteGoneRecheck = time.Hour
	remoteFailFast    = 10 * time.Second // after a failure, requests fail at once for this long
	remoteCallTimeout = 30 * time.Second
	remoteBodyLimit   = 6 << 20 // the file editor sends up to 5 MB
	remoteSocketLimit = 8 << 20 // the console history can be large
)

// remoteEntry is a shared server with what this panel last heard of it.
type remoteEntry struct {
	rs       store.RemoteServer
	snapshot map[string]any // the server JSON from the owner's last answer
	failures int
	nextPoll time.Time
	lastFail time.Time
	saved    time.Time // last_ok_at written
}

// remoteRegistry keeps the shared servers in memory: every /servers/{id}
// request asks whether id is one of them.
type remoteRegistry struct {
	mu      sync.Mutex
	loaded  bool
	m       map[string]*remoteEntry
	clients [2]*http.Client // by allow_private
}

func newRemoteRegistry() *remoteRegistry { return &remoteRegistry{m: map[string]*remoteEntry{}} }

func (s *Server) loadRemotes(ctx context.Context) error {
	reg := s.remotes
	reg.mu.Lock()
	if reg.loaded {
		reg.mu.Unlock()
		return nil
	}
	reg.mu.Unlock()
	list, err := s.store.RemoteServers(ctx)
	if err != nil {
		return err
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if !reg.loaded {
		for _, rs := range list {
			reg.m[rs.ID] = &remoteEntry{rs: *rs}
		}
		reg.loaded = true
	}
	return nil
}

// remote returns a copy of a shared server and its snapshot; ok false when
// id is not one.
func (s *Server) remote(ctx context.Context, id string) (remoteEntry, bool) {
	if err := s.loadRemotes(ctx); err != nil {
		s.log.Warn("load shared servers", "err", err)
		return remoteEntry{}, false
	}
	s.remotes.mu.Lock()
	defer s.remotes.mu.Unlock()
	e := s.remotes.m[id]
	if e == nil {
		return remoteEntry{}, false
	}
	return *e, true
}

func (s *Server) remoteList(ctx context.Context) []remoteEntry {
	if err := s.loadRemotes(ctx); err != nil {
		s.log.Warn("load shared servers", "err", err)
		return nil
	}
	s.remotes.mu.Lock()
	defer s.remotes.mu.Unlock()
	out := make([]remoteEntry, 0, len(s.remotes.m))
	for _, e := range s.remotes.m {
		out = append(out, *e)
	}
	slices.SortFunc(out, func(a, b remoteEntry) int { return strings.Compare(a.rs.Name+a.rs.ID, b.rs.Name+b.rs.ID) })
	return out
}

func (s *Server) remoteClient(allowPrivate bool) *http.Client {
	reg := s.remotes
	reg.mu.Lock()
	defer reg.mu.Unlock()
	i := 0
	if allowPrivate {
		i = 1
	}
	if reg.clients[i] == nil {
		reg.clients[i] = notifier.OutboundClient(allowPrivate, nil)
	}
	return reg.clients[i]
}

// ---- rights on this panel ----

// localRemoteRights is what u may do on a shared server here: admins every
// right the owner shares, others what an admin granted them. Roles give
// nothing on a shared server. The owner intersects this with the share again.
func (s *Server) localRemoteRights(ctx context.Context, u *store.User, rs *store.RemoteServer) []string {
	if u == nil {
		return []string{}
	}
	var mine []string
	if u.Role == store.RoleAdmin {
		mine = federation.SharableRights
	} else {
		g, err := s.store.RemoteGrantFor(ctx, rs.ID, u.ID)
		if err != nil {
			s.log.Warn("read shared server grant", "server", rs.ID, "user", u.ID, "err", err)
			return []string{}
		}
		mine = g
	}
	out := []string{}
	for _, r := range store.NormalizeRights(mine) {
		if slices.Contains(rs.Rights, r) && slices.Contains(federation.SharableRights, r) {
			out = append(out, r)
		}
	}
	return out
}

// ---- the server JSON ----

func remoteMessage(rs *store.RemoteServer) string {
	who := rs.OwnerName
	if who == "" {
		who = hostOf(rs.OwnerURL)
	}
	switch rs.Status {
	case store.RemoteRevoked:
		return "The owner stopped sharing this server. Remove it from your list."
	case store.RemotePaused:
		return "The owner paused sharing this server. It comes back when they resume it."
	case store.RemoteExpired:
		return "This share has expired. Ask the owner for a new code."
	case store.RemoteUnreachable:
		return "Can't reach " + who + " (" + hostOf(rs.OwnerURL) + "). Craterium tries again on its own."
	case store.RemoteVersion:
		return who + " runs a Craterium version that cannot share servers with this one. Update the older panel."
	}
	return ""
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// remoteView is the server JSON for a shared server: the owner's last answer
// with this panel's id, category and the user's rights, or a placeholder.
func (s *Server) remoteView(e *remoteEntry, rights []string, fresh map[string]any) map[string]any {
	m := map[string]any{}
	src := fresh
	if src == nil {
		src = e.snapshot
	}
	for k, v := range src {
		m[k] = v
	}
	if len(m) == 0 {
		m = map[string]any{
			"name": e.rs.Name, "runtime": "docker", "software": "", "kind": "server", "mc_version": "", "build": "", "memory_mb": 0, "port": 0,
			"hostname": "", "java_major": 0, "install_state": "installed", "install_error": "", "started_at": nil, "created_at": e.rs.CreatedAt,
			"address": "", "players": -1, "max_players": -1, "extra_ports": []any{}, "cpu_limit": 0, "disk": nil,
		}
	}
	if e.rs.Status != store.RemoteOK {
		m["state"] = "unknown"
		m["players"] = -1
	}
	if _, ok := m["state"]; !ok {
		m["state"] = "unknown"
	}
	// what the owner answered was already narrowed to the forwarded rights;
	// the snapshot was not
	if got, ok := m["rights"].([]any); ok && fresh != nil {
		keep := []string{}
		for _, x := range got {
			if r, ok := x.(string); ok && slices.Contains(rights, r) {
				keep = append(keep, r)
			}
		}
		rights = keep
	}
	switch e.rs.Status {
	case store.RemoteRevoked, store.RemoteExpired, store.RemoteVersion, store.RemotePaused:
		// nothing works until the owner acts: no buttons
		rights = []string{}
	}
	who := e.rs.OwnerName
	if who == "" {
		who = hostOf(e.rs.OwnerURL)
	}
	m["id"] = e.rs.ID
	m["node_id"] = ""
	m["node_name"] = who
	m["category"] = e.rs.Category
	m["default_server"] = false
	m["sleep"] = m["sleep"] == true
	m["rights"] = rights
	m["shared"] = map[string]any{
		"owner_name": who, "owner_url": e.rs.OwnerURL, "status": e.rs.Status, "message": remoteMessage(&e.rs), "last_ok_at": e.rs.LastOKAt,
	}
	return m
}

// ---- requests for a shared server ----

// remoteServers serves /api/v1/servers/{id}/... for shared servers; every
// other request goes on.
func (s *Server) remoteServers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := serverIDFromPath(r.URL.Path)
		if id == "" || id == "bulk" {
			next.ServeHTTP(w, r)
			return
		}
		e, ok := s.remote(r.Context(), id)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		if shareFromCtx(r.Context()) != nil {
			problem(w, http.StatusNotFound, "Server not found.")
			return
		}
		if tokenFrom(r) != nil {
			problem(w, http.StatusForbidden, "API tokens cannot use servers shared by another panel. Sign in to the panel.")
			return
		}
		rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/servers/"+id), "/")
		u := userFrom(r)
		if rest == "access" || strings.HasPrefix(rest, "access/") {
			if u.Role != store.RoleAdmin {
				problem(w, http.StatusForbidden, "You do not have permission to do this.")
				return
			}
			s.remoteAccess(w, r, &e, strings.TrimPrefix(strings.TrimPrefix(rest, "access"), "/"))
			return
		}
		rights := s.localRemoteRights(r.Context(), u, &e.rs)
		if len(rights) == 0 && u.Role != store.RoleAdmin {
			problem(w, http.StatusNotFound, "Server not found.")
			return
		}
		if !federation.Allowed(r.Method, rest) {
			problem(w, http.StatusForbidden, "This is not available for servers shared by another panel. Open it on "+hostOf(e.rs.OwnerURL)+".")
			return
		}
		if federation.Socket(rest) && r.Method == http.MethodGet {
			s.proxyRemoteSocket(w, r, &e, rest, rights)
			return
		}
		s.proxyRemote(w, r, &e, rest, rights)
	})
}

// remoteRequest builds a request to the owner for this panel's user.
func (s *Server) remoteRequest(ctx context.Context, rs *store.RemoteServer, method, p, query string, body io.Reader, rights []string, u *store.User) (*http.Request, error) {
	target := strings.TrimRight(rs.OwnerURL, "/") + p
	if query != "" {
		target += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+rs.Credential)
	req.Header.Set("Accept", "application/json")
	req.Header.Set(federation.HeaderVersion, strconv.Itoa(federation.Version))
	req.Header.Set(federation.HeaderRights, strings.Join(rights, ","))
	if u != nil {
		name := u.DisplayName
		if name == "" {
			name = u.Username
		}
		req.Header.Set(federation.HeaderUser, oneLine(name, 64))
	}
	req.Header.Set("User-Agent", "Craterium/"+s.version+" (shared server)")
	return req, nil
}

// remoteState reads a refusal of the owner: the share's state, or a version
// it does not speak ("" = neither).
func remoteState(res *http.Response) string {
	switch res.Header.Get(federation.HeaderShare) {
	case federation.StateRevoked:
		return store.RemoteRevoked
	case federation.StatePaused:
		return store.RemotePaused
	case federation.StateExpired:
		return store.RemoteExpired
	}
	if res.StatusCode == http.StatusBadRequest && res.Header.Get(federation.HeaderSupported) != "" {
		return store.RemoteVersion
	}
	if v, err := strconv.Atoi(res.Header.Get(federation.HeaderVersion)); err == nil && !federation.Supports(v) && res.StatusCode >= 400 {
		return store.RemoteVersion
	}
	return ""
}

// setRemoteStatus records what a contact with the owner said and saves it
// when it changed (or, while it works, every few minutes).
func (s *Server) setRemoteStatus(id, status, detail string, apply func(rs *store.RemoteServer, e *remoteEntry)) {
	reg := s.remotes
	reg.mu.Lock()
	e := reg.m[id]
	if e == nil {
		reg.mu.Unlock()
		return
	}
	now := time.Now()
	changed := e.rs.Status != status || e.rs.StatusDetail != detail
	e.rs.Status, e.rs.StatusDetail = status, detail
	switch status {
	case store.RemoteOK:
		e.failures = 0
		e.lastFail = time.Time{}
		t := now.UTC().Truncate(time.Second)
		e.rs.LastOKAt = &t
		e.nextPoll = now.Add(remotePollEvery)
	case store.RemoteUnreachable:
		e.failures++
		e.lastFail = now
		back := min(remotePollEvery<<min(e.failures-1, 10), remoteBackoffMax)
		// spread the retries of many shared servers
		e.nextPoll = now.Add(back + time.Duration(rand.Int64N(int64(back/4)+1)))
	case store.RemotePaused:
		e.nextPoll = now.Add(2 * time.Minute)
	default: // revoked, expired, version: nothing changes until someone acts
		e.nextPoll = now.Add(remoteGoneRecheck)
	}
	if apply != nil {
		before := e.rs
		apply(&e.rs, e)
		changed = changed || before.Name != e.rs.Name || before.OwnerName != e.rs.OwnerName || before.OwnerVersion != e.rs.OwnerVersion ||
			!slices.Equal(before.Rights, e.rs.Rights)
	}
	save := changed || status == store.RemoteOK && now.Sub(e.saved) > 5*time.Minute
	if save {
		e.saved = now
	}
	rs := e.rs
	reg.mu.Unlock()
	if save {
		if err := s.store.UpdateRemoteStatus(context.Background(), &rs); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.log.Warn("save shared server status", "server", id, "err", err)
		}
	}
}

// remoteGone answers a request the owner refused for the share's state.
func (s *Server) remoteGone(w http.ResponseWriter, e *remoteEntry, state string) {
	rs := e.rs
	rs.Status = state
	status := http.StatusGone
	if state == store.RemotePaused {
		status = http.StatusForbidden
	} else if state == store.RemoteVersion {
		status = http.StatusConflict
	}
	problem(w, status, remoteMessage(&rs))
}

func (s *Server) remoteUnreachable(w http.ResponseWriter, e *remoteEntry) {
	rs := e.rs
	rs.Status = store.RemoteUnreachable
	problem(w, http.StatusBadGateway, remoteMessage(&rs))
}

// proxyRemote passes one request on to the owner and its answer back.
func (s *Server) proxyRemote(w http.ResponseWriter, r *http.Request, e *remoteEntry, rest string, rights []string) {
	switch e.rs.Status {
	case store.RemoteRevoked, store.RemoteExpired, store.RemoteVersion:
		if rest == "" && r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, s.remoteView(e, rights, nil))
			return
		}
		s.remoteGone(w, e, e.rs.Status)
		return
	case store.RemoteUnreachable:
		if time.Since(e.lastFail) < remoteFailFast {
			if rest == "" && r.Method == http.MethodGet {
				writeJSON(w, http.StatusOK, s.remoteView(e, rights, nil))
				return
			}
			s.remoteUnreachable(w, e)
			return
		}
	}
	ctx := r.Context()
	if rest != "files/download" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, remoteCallTimeout)
		defer cancel()
	}
	var body io.Reader
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if r.ContentLength > remoteBodyLimit {
			problem(w, http.StatusRequestEntityTooLarge, "The request is too large.")
			return
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, remoteBodyLimit+1))
		if err != nil || len(b) > remoteBodyLimit {
			problem(w, http.StatusRequestEntityTooLarge, "The request is too large.")
			return
		}
		body = bytes.NewReader(b)
	}
	p := "/api/v1/servers/" + e.rs.RemoteID
	if rest != "" {
		p += "/" + rest
	}
	req, err := s.remoteRequest(ctx, &e.rs, r.Method, p, r.URL.RawQuery, body, rights, userFrom(r))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	res, err := s.remoteClient(e.rs.AllowPrivate).Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return // the browser went away
		}
		s.setRemoteStatus(e.rs.ID, store.RemoteUnreachable, safeNetErr(err, e.rs.OwnerURL), nil)
		if rest == "" && r.Method == http.MethodGet {
			cur, _ := s.remote(r.Context(), e.rs.ID)
			writeJSON(w, http.StatusOK, s.remoteView(&cur, rights, nil))
			return
		}
		s.remoteUnreachable(w, e)
		return
	}
	defer res.Body.Close()
	if st := remoteState(res); st != "" {
		s.setRemoteStatus(e.rs.ID, st, "", nil)
		cur, _ := s.remote(r.Context(), e.rs.ID)
		if rest == "" && r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, s.remoteView(&cur, rights, nil))
			return
		}
		s.remoteGone(w, &cur, st)
		return
	}
	if e.rs.Status != store.RemoteOK && res.StatusCode < 500 {
		s.setRemoteStatus(e.rs.ID, store.RemoteOK, "", nil)
		e.rs.Status = store.RemoteOK
	}
	// the server itself (and power, which answers with it): this panel's id
	if (rest == "" || rest == "power") && res.StatusCode == http.StatusOK && strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		var m map[string]any
		if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&m); err != nil {
			problem(w, http.StatusBadGateway, "The owner's panel sent an answer Craterium could not read.")
			return
		}
		if rest == "" {
			s.setRemoteStatus(e.rs.ID, store.RemoteOK, "", func(rs *store.RemoteServer, cur *remoteEntry) {
				cur.snapshot = m
				if n, ok := m["name"].(string); ok && n != "" {
					rs.Name = n
				}
			})
		}
		writeJSON(w, http.StatusOK, s.remoteView(e, rights, m))
		return
	}
	for _, h := range []string{"Content-Type", "Content-Disposition", "Content-Length", "Retry-After"} {
		if v := res.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

// safeNetErr describes a failed connection without the URL's path.
func safeNetErr(err error, ownerURL string) string {
	if errors.Is(err, notifier.ErrBlocked) {
		return hostOf(ownerURL) + " is a private or local address. Remove the server and add it again with \"The owner is on my network\" turned on."
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return hostOf(ownerURL) + " did not answer in time."
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return hostOf(ownerURL) + ": " + err.Error()
}

// proxyRemoteSocket connects the browser's console or chat to the owner's.
// It closes when either side does, when the owner ends the share, and when
// a check every 30 s finds the user's session or rights here changed.
func (s *Server) proxyRemoteSocket(w http.ResponseWriter, r *http.Request, e *remoteEntry, rest string, rights []string) {
	switch e.rs.Status {
	case store.RemoteRevoked, store.RemoteExpired, store.RemoteVersion:
		s.remoteGone(w, e, e.rs.Status)
		return
	}
	u := userFrom(r)
	ss := sessionFrom(r)
	if ss == nil || u == nil {
		problem(w, http.StatusUnauthorized, "Sign in first.")
		return
	}
	target, err := url.Parse(strings.TrimRight(e.rs.OwnerURL, "/") + "/api/v1/servers/" + e.rs.RemoteID + "/" + rest)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if target.Scheme == "https" {
		target.Scheme = "wss"
	} else {
		target.Scheme = "ws"
	}
	req, _ := s.remoteRequest(r.Context(), &e.rs, http.MethodGet, "", "", nil, rights, u)
	dctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	up, res, err := websocket.Dial(dctx, target.String(), &websocket.DialOptions{HTTPClient: s.remoteClient(e.rs.AllowPrivate), HTTPHeader: req.Header})
	cancel()
	if err != nil {
		if res != nil {
			if st := remoteState(res); st != "" {
				s.setRemoteStatus(e.rs.ID, st, "", nil)
				s.remoteGone(w, e, st)
				return
			}
			problem(w, res.StatusCode, "The owner's panel refused the console ("+strconv.Itoa(res.StatusCode)+").")
			return
		}
		if r.Context().Err() == nil {
			s.setRemoteStatus(e.rs.ID, store.RemoteUnreachable, safeNetErr(err, e.rs.OwnerURL), nil)
		}
		s.remoteUnreachable(w, e)
		return
	}
	defer up.CloseNow()
	up.SetReadLimit(remoteSocketLimit)
	down := s.acceptSocket(w, r)
	if down == nil {
		return
	}
	defer down.CloseNow()
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	pump := func(from, to *websocket.Conn) {
		defer stop()
		for {
			typ, data, err := from.Read(ctx)
			if err != nil {
				return
			}
			if err := to.Write(ctx, typ, data); err != nil {
				return
			}
		}
	}
	go pump(up, down)
	go pump(down, up)
	check := time.NewTicker(30 * time.Second)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			// the owner closed (revoked, rights changed, server gone) or the browser left
			down.Close(websocket.StatusGoingAway, "the owner's panel closed the connection")
			up.Close(websocket.StatusNormalClosure, "")
			return
		case <-check.C:
			if !s.remoteStillAllowed(context.WithoutCancel(r.Context()), ss, u, e.rs.ID, rights) {
				down.Close(websocket.StatusPolicyViolation, "signed out or rights changed")
				up.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}
}

// remoteStillAllowed reports whether the session is still signed in and the
// user's rights on the shared server here are what they were.
func (s *Server) remoteStillAllowed(ctx context.Context, ss *store.Session, u *store.User, id string, had []string) bool {
	cur, err := s.store.SessionByHash(ctx, ss.TokenHash)
	if err != nil || cur.MFAPending || cur.UserID != u.ID {
		return false
	}
	now, err := s.store.UserByID(ctx, u.ID)
	if err != nil {
		return false
	}
	e, ok := s.remote(ctx, id)
	if !ok {
		return false
	}
	return slices.Equal(s.localRemoteRights(ctx, now, &e.rs), had)
}

// ---- polling the owners ----

// RunSharing polls the owners of shared servers until ctx ends: each one
// every 30 s while it answers, backing off up to 15 minutes while it does
// not, and once an hour after it stopped sharing.
func (s *Server) RunSharing(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	sem := make(chan struct{}, 4)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		var wg sync.WaitGroup
		for _, e := range s.remoteList(ctx) {
			if now.Before(e.nextPoll) {
				continue
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(id string) {
				defer wg.Done()
				defer func() { <-sem }()
				s.pollRemote(ctx, id)
			}(e.rs.ID)
		}
		wg.Wait()
	}
}

// pollRemote asks the owner for the share and its server once.
func (s *Server) pollRemote(ctx context.Context, id string) {
	e, ok := s.remote(ctx, id)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := s.remoteRequest(ctx, &e.rs, http.MethodGet, "/api/v1/federation/share", "", nil, federation.SharableRights, nil)
	if err != nil {
		return
	}
	res, err := s.remoteClient(e.rs.AllowPrivate).Do(req)
	if err != nil {
		if ctx.Err() == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			s.setRemoteStatus(id, store.RemoteUnreachable, safeNetErr(err, e.rs.OwnerURL), nil)
		}
		return
	}
	defer res.Body.Close()
	if st := remoteState(res); st != "" {
		s.setRemoteStatus(id, st, "", nil)
		return
	}
	if res.StatusCode != http.StatusOK {
		s.setRemoteStatus(id, store.RemoteUnreachable, hostOf(e.rs.OwnerURL)+" answered "+strconv.Itoa(res.StatusCode)+".", nil)
		return
	}
	var out struct {
		Share struct {
			Label  string   `json:"label"`
			Rights []string `json:"rights"`
		} `json:"share"`
		Server map[string]any `json:"server"`
		Panel  struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"panel"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil || out.Server == nil {
		s.setRemoteStatus(id, store.RemoteUnreachable, hostOf(e.rs.OwnerURL)+" sent an answer Craterium could not read.", nil)
		return
	}
	s.setRemoteStatus(id, store.RemoteOK, "", func(rs *store.RemoteServer, cur *remoteEntry) {
		cur.snapshot = out.Server
		rs.Rights = store.NormalizeRights(out.Share.Rights)
		if n, ok := out.Server["name"].(string); ok && n != "" {
			rs.Name = oneLine(n, 64)
		}
		if out.Panel.Name != "" {
			rs.OwnerName = oneLine(out.Panel.Name, 64)
		}
		rs.OwnerVersion = oneLine(out.Panel.Version, 32)
	})
}

// ---- admin API: adding and removing shared servers ----

type remoteServerView struct {
	*store.RemoteServer
	Message string `json:"message"`
}

func viewRemote(rs store.RemoteServer) remoteServerView {
	return remoteServerView{RemoteServer: &rs, Message: remoteMessage(&rs)}
}

// GET /shared-servers
func (s *Server) listRemoteServers(w http.ResponseWriter, r *http.Request) {
	out := []remoteServerView{}
	for _, e := range s.remoteList(r.Context()) {
		out = append(out, viewRemote(e.rs))
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /shared-servers {code, allow_private}: checks the owner's address
// and federation version, claims the code and keeps the credential.
func (s *Server) addRemoteServer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code         string `json:"code"`
		AllowPrivate bool   `json:"allow_private"`
	}
	if !decode(w, r, &in) {
		return
	}
	code, err := federation.ParseCode(in.Code)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, upperFirst(err.Error()))
		return
	}
	owner, _ := url.Parse(code.URL)
	host := owner.Host
	if err := notifier.CheckScheme(owner, in.AllowPrivate); err != nil {
		problem(w, http.StatusUnprocessableEntity, "The owner's panel is at "+code.URL+", without https. Craterium only connects to it like that when it is on your own network: turn on \"The owner is on my network\".")
		return
	}
	if err := notifier.CheckURL(code.URL, in.AllowPrivate); err != nil {
		problem(w, http.StatusUnprocessableEntity, "The owner's panel is at "+host+", a private or local address. If it is on your own network, turn on \"The owner is on my network\".")
		return
	}
	base := strings.TrimRight(code.URL, "/")
	client := s.remoteClient(in.AllowPrivate)
	ctx, cancel := context.WithTimeout(r.Context(), remoteCallTimeout)
	defer cancel()

	// 1. the versions: refuse before the code is used up
	var info struct {
		Federation    int    `json:"federation"`
		MinFederation int    `json:"min_federation"`
		Name          string `json:"name"`
		Version       string `json:"version"`
	}
	ireq, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/federation/info", nil)
	ireq.Header.Set("Accept", "application/json")
	ires, err := client.Do(ireq)
	if err != nil {
		problem(w, http.StatusBadGateway, "Can't reach the owner's panel: "+safeNetErr(err, code.URL))
		return
	}
	ierr := func() error {
		defer ires.Body.Close()
		if ires.StatusCode != http.StatusOK {
			return fmt.Errorf("%d", ires.StatusCode)
		}
		return json.NewDecoder(io.LimitReader(ires.Body, 64<<10)).Decode(&info)
	}()
	if ierr != nil || info.Federation == 0 {
		problem(w, http.StatusBadGateway, host+" does not answer like a Craterium panel that can share servers. It may run an older Craterium: ask the owner to update.")
		return
	}
	if info.Federation < federation.MinVersion {
		problem(w, http.StatusConflict, host+" runs an older Craterium ("+oneLine(info.Version, 32)+") that cannot share servers with this one. Ask the owner to update.")
		return
	}
	if info.MinFederation > federation.Version {
		problem(w, http.StatusConflict, host+" runs a newer Craterium ("+oneLine(info.Version, 32)+") that no longer shares servers with this one. Update this panel.")
		return
	}

	// 2. the claim
	e, _ := s.settings(r.Context())
	reqBody, _ := json.Marshal(map[string]any{
		"share_id": code.ShareID, "secret": code.Secret, "name": e.InstanceName, "url": s.publicURL(r), "federation": federation.Version,
	})
	creq, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/federation/claim", bytes.NewReader(reqBody))
	creq.Header.Set("Content-Type", "application/json")
	creq.Header.Set("Accept", "application/json")
	cres, err := client.Do(creq)
	if err != nil {
		problem(w, http.StatusBadGateway, "Can't reach the owner's panel: "+safeNetErr(err, code.URL))
		return
	}
	defer cres.Body.Close()
	var claim struct {
		Credential string   `json:"credential"`
		ServerID   string   `json:"server_id"`
		ServerName string   `json:"server_name"`
		Rights     []string `json:"rights"`
		Detail     string   `json:"detail"`
		Panel      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"panel"`
	}
	_ = json.NewDecoder(io.LimitReader(cres.Body, 64<<10)).Decode(&claim)
	switch {
	case cres.StatusCode == http.StatusTooManyRequests:
		problem(w, http.StatusTooManyRequests, host+" got too many share codes at once. Wait a minute and try again.")
		return
	case cres.StatusCode != http.StatusOK:
		msg := oneLine(claim.Detail, 300)
		if msg == "" {
			msg = "It answered " + strconv.Itoa(cres.StatusCode) + "."
		}
		problem(w, http.StatusUnprocessableEntity, host+" did not accept the code. "+msg)
		return
	case !federation.LooksLikeCredential(claim.Credential) || claim.ServerID == "" || len(claim.ServerID) > 64 || strings.ContainsAny(claim.ServerID, "/?#%"):
		problem(w, http.StatusBadGateway, host+" sent an answer Craterium could not read.")
		return
	}
	rs := &store.RemoteServer{
		OwnerURL: base, OwnerName: oneLine(claim.Panel.Name, 64), OwnerVersion: oneLine(claim.Panel.Version, 32), RemoteID: claim.ServerID,
		ShareID: code.ShareID, Credential: claim.Credential, CredentialHint: claim.Credential[:len(federation.CredentialPrefix)+6],
		AllowPrivate: in.AllowPrivate, Rights: store.NormalizeRights(claim.Rights), Name: oneLine(claim.ServerName, 64),
		Status: store.RemoteOK, CreatedBy: userFrom(r).ID,
	}
	if rs.OwnerName == "" {
		rs.OwnerName = host
	}
	if err := s.store.CreateRemoteServer(r.Context(), rs); err != nil {
		if errors.Is(err, store.ErrConflict) {
			problem(w, http.StatusConflict, "This shared server is already in your list.")
			return
		}
		s.internal(w, r, err)
		return
	}
	if err := s.loadRemotes(r.Context()); err == nil {
		s.remotes.mu.Lock()
		s.remotes.m[rs.ID] = &remoteEntry{rs: *rs}
		s.remotes.mu.Unlock()
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "shared.added", rs.ID, rs.Name+" from "+rs.OwnerName+" ("+host+")")
	s.pollRemote(context.WithoutCancel(r.Context()), rs.ID)
	cur, _ := s.remote(r.Context(), rs.ID)
	writeJSON(w, http.StatusCreated, viewRemote(cur.rs))
}

// PATCH /shared-servers/{id} {category}: this panel's own grouping.
func (s *Server) updateRemoteServer(w http.ResponseWriter, r *http.Request) {
	e, ok := s.remote(r.Context(), chi.URLParam(r, "id"))
	if !ok {
		problem(w, http.StatusNotFound, "No such shared server.")
		return
	}
	var in struct {
		Category string `json:"category"`
	}
	if !decode(w, r, &in) {
		return
	}
	c, msg := cleanCategory(in.Category)
	if msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}
	if err := s.store.SetRemoteCategory(r.Context(), e.rs.ID, c); err != nil {
		s.internal(w, r, err)
		return
	}
	s.remotes.mu.Lock()
	if cur := s.remotes.m[e.rs.ID]; cur != nil {
		cur.rs.Category = c
		e.rs = cur.rs
	}
	s.remotes.mu.Unlock()
	s.store.Audit(r.Context(), userFrom(r).ID, "shared.updated", e.rs.ID, "category "+c)
	writeJSON(w, http.StatusOK, viewRemote(e.rs))
}

// DELETE /shared-servers/{id}: tells the owner (best effort, so its admin
// sees the share is gone) and forgets the server and its grants here.
func (s *Server) deleteRemoteServer(w http.ResponseWriter, r *http.Request) {
	e, ok := s.remote(r.Context(), chi.URLParam(r, "id"))
	if !ok {
		problem(w, http.StatusNotFound, "No such shared server.")
		return
	}
	if e.rs.Status != store.RemoteRevoked && e.rs.Status != store.RemoteExpired {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		if req, err := s.remoteRequest(ctx, &e.rs, http.MethodDelete, "/api/v1/federation/share", "", nil, nil, userFrom(r)); err == nil {
			if res, err := s.remoteClient(e.rs.AllowPrivate).Do(req); err == nil {
				res.Body.Close()
			}
		}
		cancel()
	}
	if err := s.store.DeleteRemoteServer(r.Context(), e.rs.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internal(w, r, err)
		return
	}
	s.remotes.mu.Lock()
	delete(s.remotes.m, e.rs.ID)
	s.remotes.mu.Unlock()
	s.store.Audit(r.Context(), userFrom(r).ID, "shared.removed", e.rs.ID, e.rs.Name+" from "+e.rs.OwnerName)
	w.WriteHeader(http.StatusNoContent)
}

// ---- local access to a shared server (the Access card) ----

// remoteAccess answers GET /servers/{id}/access and PUT|DELETE
// /servers/{id}/access/{user} for a shared server, in the shape of the
// local ones (access.go), so the Access card works unchanged. Roles give
// nothing here; rights the owner does not share are locked.
func (s *Server) remoteAccess(w http.ResponseWriter, r *http.Request, e *remoteEntry, userID string) {
	ceiling := e.rs.Rights
	locked := []string{}
	for _, x := range store.Rights {
		if !slices.Contains(ceiling, x) || !slices.Contains(federation.SharableRights, x) {
			locked = append(locked, x)
		}
	}
	effective := func(rights []string) []string {
		out := []string{}
		for _, x := range rights {
			if slices.Contains(ceiling, x) {
				out = append(out, x)
			}
		}
		return out
	}
	switch {
	case userID == "" && r.Method == http.MethodGet:
		grants, err := s.store.RemoteGrants(r.Context(), e.rs.ID)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		users, err := s.store.ListUsers(r.Context())
		if err != nil {
			s.internal(w, r, err)
			return
		}
		byID := map[string]*store.User{}
		for _, u := range users {
			byID[u.ID] = u
		}
		out := []grantView{}
		for _, g := range grants {
			if u := byID[g.UserID]; u != nil {
				out = append(out, grantView{UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: u.Role, Restricted: u.Restricted,
					Rights: g.Rights, Effective: effective(g.Rights), UpdatedAt: g.UpdatedAt})
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"grants":        out,
			"role_rights":   map[string][]string{store.RoleAdmin: effective(federation.SharableRights), store.RoleOperator: {}, store.RoleViewer: {}},
			"native_locked": locked,
			"shared":        map[string]string{"owner_name": e.rs.OwnerName},
		})
	case userID != "" && !strings.Contains(userID, "/") && (r.Method == http.MethodPut || r.Method == http.MethodDelete):
		target, err := s.store.UserByID(r.Context(), userID)
		if errors.Is(err, store.ErrNotFound) {
			problem(w, http.StatusNotFound, "User not found.")
			return
		} else if err != nil {
			s.internal(w, r, err)
			return
		}
		var rights []string
		if r.Method == http.MethodPut {
			var in struct {
				Rights []string `json:"rights"`
			}
			if !decode(w, r, &in) {
				return
			}
			for _, x := range in.Rights {
				if !store.ValidRight(x) {
					problem(w, http.StatusUnprocessableEntity, "Unknown right: "+x+".")
					return
				}
				if !slices.Contains(ceiling, x) {
					problem(w, http.StatusUnprocessableEntity, "The owner does not share "+x+" for this server.")
					return
				}
			}
			if len(in.Rights) > 0 {
				rights = store.NormalizeRights(append(in.Rights, store.RightView))
				if slices.Contains(rights, store.RightFilesWrite) && slices.Contains(ceiling, store.RightSecrets) {
					rights = store.NormalizeRights(append(rights, store.RightSecrets))
				}
			}
		}
		if len(rights) > 0 && target.Role == store.RoleAdmin {
			problem(w, http.StatusUnprocessableEntity, "Admins already have every right the owner shares.")
			return
		}
		if err := s.store.SetRemoteGrant(r.Context(), e.rs.ID, target.ID, rights); err != nil {
			s.internal(w, r, err)
			return
		}
		detail := target.Username + ": " + strings.Join(rights, ",")
		if len(rights) == 0 {
			detail = target.Username + ": removed"
		}
		s.store.Audit(r.Context(), userFrom(r).ID, "shared.access", e.rs.ID, detail)
		if len(rights) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusOK, grantView{UserID: target.ID, Username: target.Username, DisplayName: target.DisplayName, Role: target.Role,
			Restricted: target.Restricted, Rights: rights, Effective: effective(rights), UpdatedAt: time.Now().UTC()})
	default:
		problem(w, http.StatusNotFound, "No such endpoint.")
	}
}
