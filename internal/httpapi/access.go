package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/store"
)

// Per-server permissions (docs/decisions.md, "Per-server permissions"). The
// global role gives a fixed set of rights on every server; an admin can add
// rights for one user on one server (store.Grant). Grants only add. Every
// per-server check goes through can.

// codeRights run code as the panel's (or agent's) OS user on a native server:
// a jar written to its folder is started by the panel. Only admins have them
// there (security review H1); grants for them count on Docker servers only and
// cannot be given while the server is native.
var codeRights = []string{store.RightFilesWrite, store.RightPlugins, store.RightSFTP}

// roleHas reports whether a global role alone gives right on server v:
//   - admin: everything
//   - operator: everything except settings and resources; files.write,
//     plugins and sftp only on Docker servers
//   - viewer: view only (file reading was dropped on 2026-12-10, see
//     "Secrets in server files"; grant files.read per server)
func roleHas(role string, v *store.Server, right string) bool {
	switch role {
	case store.RoleAdmin:
		return true
	case store.RoleOperator:
		switch {
		case right == store.RightSettings, right == store.RightResources:
			return false
		case slices.Contains(codeRights, right):
			return v.Runtime == "docker"
		default:
			return store.ValidRight(right)
		}
	case store.RoleViewer:
		return right == store.RightView
	}
	return false
}

// grantHas reports whether a grant gives right on server v.
func grantHas(grant []string, v *store.Server, right string) bool {
	if !slices.Contains(grant, right) {
		return false
	}
	// a grant made while the server ran in Docker stops counting if it is
	// switched to native
	return !slices.Contains(codeRights, right) || v.Runtime == "docker"
}

// roleCounts reports whether u's role gives rights on a server where u has
// grant: always, unless u is restricted to assigned servers and has no grant
// there. Admins are never restricted.
func roleCounts(u *store.User, grant []string) bool {
	return !u.Restricted || u.Role == store.RoleAdmin || len(grant) > 0
}

// effectiveRights lists what role plus grant give u on v, in store.Rights order.
func effectiveRights(u *store.User, v *store.Server, grant []string) []string {
	out := []string{}
	byRole := roleCounts(u, grant)
	for _, r := range store.Rights {
		if byRole && roleHas(u.Role, v, r) || grantHas(grant, v, r) {
			out = append(out, r)
		}
	}
	// files.write implies secrets (userCan)
	if slices.Contains(out, store.RightFilesWrite) && !slices.Contains(out, store.RightSecrets) {
		out = store.NormalizeRights(append(out, store.RightSecrets))
	}
	return out
}

// userCan is the one permission check for actions on a server. With ctx of
// a request made with an API token, the token's scope narrows the rights.
func (s *Server) userCan(ctx context.Context, u *store.User, v *store.Server, right string) bool {
	if u == nil || v == nil {
		return false
	}
	if p := shareFromCtx(ctx); p != nil {
		// another panel through a share: the share's rights only, never a user's
		return slices.Contains(s.shareRights(ctx, p, v), right)
	}
	if t := tokenFromCtx(ctx); t != nil && t.UserID == u.ID && !t.Allows(v.ID, right) {
		return false
	}
	if !u.Restricted && roleHas(u.Role, v, right) || u.Role == store.RoleAdmin {
		return true
	}
	g, err := s.store.GrantFor(ctx, v.ID, u.ID)
	if err != nil {
		s.log.Warn("read grant", "server", v.ID, "user", u.ID, "err", err)
		return false
	}
	if roleCounts(u, g) && roleHas(u.Role, v, right) || grantHas(g, v, right) {
		return true
	}
	// whoever can place a plugin in the folder can read anything in it
	return right == store.RightSecrets && s.userCan(ctx, u, v, store.RightFilesWrite)
}

// can reports whether the signed-in user has right on server v.
func (s *Server) can(r *http.Request, v *store.Server, right string) bool {
	return s.userCan(r.Context(), userFrom(r), v, right)
}

// rightsOn lists the signed-in user's rights on v (for the server JSON).
func (s *Server) rightsOn(r *http.Request, v *store.Server) []string {
	u := userFrom(r)
	if u == nil {
		return []string{}
	}
	if p := shareFromCtx(r.Context()); p != nil {
		return s.shareRights(r.Context(), p, v)
	}
	var g []string
	if u.Role != store.RoleAdmin {
		var err error
		if g, err = s.store.GrantFor(r.Context(), v.ID, u.ID); err != nil {
			s.log.Warn("read grant", "server", v.ID, "user", u.ID, "err", err)
		}
	}
	out := effectiveRights(u, v, g)
	if t := tokenFrom(r); t != nil {
		out = slices.DeleteFunc(out, func(x string) bool { return !t.Allows(v.ID, x) })
	}
	return out
}

// nativeLocked reports whether the user lacks right on v only because v runs
// natively (they would have it on a Docker server).
func (s *Server) nativeLocked(r *http.Request, v *store.Server, right string) bool {
	if v.Runtime == "docker" || !slices.Contains(codeRights, right) || s.can(r, v, right) {
		return false
	}
	d := *v
	d.Runtime = "docker"
	return s.can(r, &d, right)
}

// deny writes the 403 for a missing right.
func (s *Server) deny(w http.ResponseWriter, r *http.Request, v *store.Server, right string) {
	if s.nativeLocked(r, v, right) {
		problem(w, http.StatusForbidden, nativeFilesAdminOnly)
		return
	}
	problem(w, http.StatusForbidden, "You do not have permission to do this.")
}

// need guards a /servers/{id}/... route with a right. Handlers that need the
// server load it again; the extra read is cheap and keeps them self-contained.
func (s *Server) need(right string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v := s.loadServer(w, r)
			if v == nil {
				return
			}
			if !s.can(r, v, right) {
				s.deny(w, r, v, right)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// needAny is need with several rights, any of which lets the request in.
func (s *Server) needAny(rights ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v := s.loadServer(w, r)
			if v == nil {
				return
			}
			for _, right := range rights {
				if s.can(r, v, right) {
					next.ServeHTTP(w, r)
					return
				}
			}
			s.deny(w, r, v, rights[0])
		})
	}
}

// ---- admin API: grants of a server ----

type grantView struct {
	UserID      string   `json:"user_id"`
	Username    string   `json:"username"`
	DisplayName string   `json:"display_name"`
	Role        string   `json:"role"`
	Restricted  bool     `json:"restricted"`
	Rights      []string `json:"rights"`
	// Effective: role plus grant on this server as it runs now
	Effective []string  `json:"effective"`
	UpdatedAt time.Time `json:"updated_at"`
}

// GET /servers/{id}/access
func (s *Server) listAccess(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	grants, err := s.store.Grants(r.Context(), v.ID, "")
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
		u := byID[g.UserID]
		if u == nil {
			continue
		}
		out = append(out, grantView{UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Role: u.Role, Restricted: u.Restricted,
			Rights: g.Rights, Effective: effectiveRights(u, v, g.Rights), UpdatedAt: g.UpdatedAt})
	}
	roles := map[string][]string{}
	for _, role := range []string{store.RoleAdmin, store.RoleOperator, store.RoleViewer} {
		roles[role] = effectiveRights(&store.User{Role: role}, v, nil)
	}
	locked := []string{}
	if v.Runtime != "docker" {
		locked = codeRights
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"grants":      out,
		"role_rights": roles,
		// rights that cannot be granted on this server as it runs now
		"native_locked": locked,
	})
}

// PUT /servers/{id}/access/{user} {"rights": [...]}; an empty list removes the grant.
func (s *Server) putAccess(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	var in struct {
		Rights []string `json:"rights"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.setAccess(w, r, v, in.Rights)
}

// DELETE /servers/{id}/access/{user}
func (s *Server) deleteAccess(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	s.setAccess(w, r, v, nil)
}

func (s *Server) setAccess(w http.ResponseWriter, r *http.Request, v *store.Server, rights []string) {
	target, err := s.store.UserByID(r.Context(), chi.URLParam(r, "user"))
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "User not found.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	for _, x := range rights {
		if !store.ValidRight(x) {
			problem(w, http.StatusUnprocessableEntity, "Unknown right: "+x+".")
			return
		}
	}
	rights = store.NormalizeRights(rights)
	if len(rights) > 0 && target.Role == store.RoleAdmin {
		problem(w, http.StatusUnprocessableEntity, "Admins already have every right on every server.")
		return
	}
	if v.Runtime != "docker" {
		var bad []string
		for _, x := range rights {
			if slices.Contains(codeRights, x) {
				bad = append(bad, x)
			}
		}
		if len(bad) > 0 {
			problem(w, http.StatusUnprocessableEntity, "This server runs natively, as the panel's own user: "+strings.Join(bad, ", ")+
				" would let "+target.Username+" place code the panel runs, which could take over the panel. Only admins have that on native servers. Switch the server to Docker (Settings, Runtime) to grant it.")
			return
		}
	}
	if err := s.store.SetGrant(r.Context(), v.ID, target.ID, rights); err != nil {
		s.internal(w, r, err)
		return
	}
	detail := target.Username + ": " + strings.Join(rights, ",")
	if len(rights) == 0 {
		detail = target.Username + ": removed"
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "server.access", v.ID, detail)
	if len(rights) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, grantView{UserID: target.ID, Username: target.Username, DisplayName: target.DisplayName, Role: target.Role,
		Restricted: target.Restricted, Rights: rights, Effective: effectiveRights(target, v, rights), UpdatedAt: time.Now().UTC()})
}

// serverVisible guards every /api/v1/servers/{id}/... route: a user who
// cannot view that server gets the same 404 as for an id that does not
// exist, so restricted users learn nothing about other servers. Routes that
// need more than view still check it themselves.
func (s *Server) serverVisible(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := serverIDFromPath(r.URL.Path)
		if id == "" {
			next.ServeHTTP(w, r)
			return
		}
		v, err := s.store.Server(r.Context(), id)
		if err != nil {
			next.ServeHTTP(w, r) // the handler answers: 404 for an unknown id
			return
		}
		if !s.can(r, v, store.RightView) {
			problem(w, http.StatusNotFound, "Server not found.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// serverIDFromPath returns {id} of /api/v1/servers/{id}[/...], or "".
func serverIDFromPath(p string) string {
	rest, ok := strings.CutPrefix(p, "/api/v1/servers/")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	return id
}

// visibleServers keeps the servers of list the signed-in user can view.
func (s *Server) visibleServers(r *http.Request, list []*store.Server) []*store.Server {
	return slices.DeleteFunc(slices.Clone(list), func(v *store.Server) bool { return !s.can(r, v, store.RightView) })
}

// limited reports whether the signed-in user may not see every server (a
// restricted user, or an API token limited to some servers).
func (s *Server) limited(r *http.Request) bool {
	u := userFrom(r)
	if u == nil {
		return true
	}
	if u.Restricted && u.Role != store.RoleAdmin {
		return true
	}
	t := tokenFrom(r)
	return t != nil && len(t.Servers) > 0
}
