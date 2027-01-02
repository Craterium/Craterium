package httpapi

// A server's own MariaDB (pkg/serverdb) and the panel's phpMyAdmin
// (internal/phpmyadmin). See docs/decisions.md, "Databases".
//
//	GET    /servers/{id}/database             everyone: state; with the database right also the credentials
//	PUT    /servers/{id}/database             admins: {enabled, memory_mb, backup}
//	DELETE /servers/{id}/database             admins: {confirm: <server name>} deletes the data
//	POST   /servers/{id}/database/restart     database right
//	GET    /servers/{id}/database/logs        database right
//	POST   /servers/{id}/database/phpmyadmin  database right: a one-time sign-in token
//	GET    /settings/phpmyadmin               admins
//	PUT    /settings/phpmyadmin               admins

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/phpmyadmin"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverdb"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// SetPhpMyAdmin wires the panel's phpMyAdmin (nil: not available, no local node).
func (s *Server) SetPhpMyAdmin(p *phpmyadmin.Service) { s.pma = p }

func (s *Server) databaseRoutes(r chi.Router) {
	// the state: everyone who sees the server; credentials only with the database right
	r.Get("/servers/{id}/database", s.getDatabase)
	r.Group(func(r chi.Router) {
		r.Use(s.need(store.RightDatabase))
		r.Post("/servers/{id}/database/restart", s.restartDatabase)
		r.Get("/servers/{id}/database/logs", s.databaseLogs)
		r.Post("/servers/{id}/database/phpmyadmin", s.openPhpMyAdmin)
	})
	// turning it on or off and deleting its data change the server's setup:
	// the settings right (admins, or a grant)
	r.Group(func(r chi.Router) {
		r.Use(s.need(store.RightSettings))
		r.Put("/servers/{id}/database", s.putDatabase)
		r.Delete("/servers/{id}/database", s.deleteDatabaseData)
	})
	r.Group(func(r chi.Router) {
		r.Use(requireRole(store.RoleAdmin))
		r.Get("/settings/phpmyadmin", s.getPhpMyAdmin)
		r.Put("/settings/phpmyadmin", s.putPhpMyAdmin)
	})
}

const (
	defaultDBMemoryMB = 512
	dbEnsureTimeout   = 10 * time.Minute
)

type dbConnection struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	Password string `json:"password"`
	JDBCURL  string `json:"jdbc_url"`
	// Where it is reached from: "docker" (the server's container, by alias),
	// "native" (the node's 127.0.0.1), "panel-network" (a panel container on
	// a bridge network, by container name).
	Via string `json:"via"`
	// HostPort: the node's 127.0.0.1 port, for tools on the node (SSH tunnel).
	HostPort int `json:"host_port"`
}

type dbView struct {
	Supported   bool             `json:"supported"`
	Reason      string           `json:"reason,omitempty"`
	AgentTooOld bool             `json:"agent_too_old,omitempty"`
	Offline     bool             `json:"offline,omitempty"`
	Exists      bool             `json:"exists"`
	Enabled     bool             `json:"enabled"`
	MemoryMB    int              `json:"memory_mb"`
	Backup      bool             `json:"backup"`
	Image       string           `json:"image"`
	ImageDigest string           `json:"image_digest,omitempty"`
	CreatedAt   *time.Time       `json:"created_at,omitempty"`
	Status      *serverdb.Status `json:"status,omitempty"`
	StatusError string           `json:"status_error,omitempty"`
	CanView     bool             `json:"can_view"`
	CanManage   bool             `json:"can_manage"`
	Connection  *dbConnection    `json:"connection,omitempty"`
	PhpMyAdmin  struct {
		Enabled   bool   `json:"enabled"`
		Available bool   `json:"available"`
		Reason    string `json:"reason,omitempty"`
	} `json:"phpmyadmin"`
}

// dbRuntime returns the database side of the server's node, or why there is none.
func (s *Server) dbRuntime(v *store.Server) (nodes.Databases, string) {
	nrt := s.nodes.For(v.NodeID)
	if nrt == nil {
		return nil, "This server's node has no runtime."
	}
	db, ok := nrt.(nodes.Databases)
	if !ok {
		return nil, "This node cannot run databases."
	}
	if s.nodes.IsLocal(v.NodeID) && !nrt.HasDocker() {
		return nil, "Databases run in Docker, and Docker is not available on this node. Install and start Docker; Craterium notices it by itself."
	}
	return db, ""
}

// dbErrMessage turns a node error into a sentence for the UI.
func dbErrMessage(err error) string {
	switch {
	case errors.Is(err, nodes.ErrOffline):
		return "The node is offline."
	case errors.Is(err, nodes.ErrAgentTooOld):
		return "The agent on this node is too old for databases. Update it in Settings, Updates."
	case errors.Is(err, serverdb.ErrNoDocker):
		return "Databases run in Docker, and Docker is not available on this node."
	}
	return strings.TrimSuffix(err.Error(), ".") + "."
}

func (s *Server) dbConnection(v *store.Server, d *store.ServerDatabase) *dbConnection {
	c := &dbConnection{Database: d.Name, User: d.User, Password: d.Password, HostPort: d.HostPort}
	switch {
	case v.Runtime == "docker":
		c.Host, c.Port, c.Via = serverrt.DatabaseAlias, serverdb.Port, "docker"
	case s.nodes.IsLocal(v.NodeID) && s.rt != nil && s.dockerShared():
		c.Host, c.Port, c.Via = serverdb.ContainerName(v.ID), serverdb.Port, "panel-network"
	default:
		c.Host, c.Port, c.Via = "127.0.0.1", d.HostPort, "native"
	}
	c.JDBCURL = fmt.Sprintf("jdbc:mysql://%s:%d/%s", c.Host, c.Port, c.Database)
	return c
}

func (s *Server) dockerShared() bool {
	_, h := s.rt.Docker()
	return h.Shared
}

func (s *Server) getDatabase(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if !s.can(r, v, store.RightView) {
		s.deny(w, r, v, store.RightView)
		return
	}
	// the database right: credentials, logs, restart, phpMyAdmin
	out := dbView{MemoryMB: defaultDBMemoryMB, Backup: true, Image: serverdb.DefaultImage,
		CanView: s.can(r, v, store.RightDatabase), CanManage: s.can(r, v, store.RightSettings)}
	d, err := s.store.ServerDatabase(r.Context(), v.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internal(w, r, err)
		return
	}
	if d != nil {
		out.Exists, out.Enabled, out.MemoryMB, out.Backup = true, d.Enabled, d.MemoryMB, d.Backup
		out.Image, out.ImageDigest, out.CreatedAt = d.Image, d.ImageDigest, &d.CreatedAt
		if out.CanView {
			out.Connection = s.dbConnection(v, d)
		}
	}
	db, reason := s.dbRuntime(v)
	out.Supported, out.Reason = db != nil, reason
	if db != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		// also asked while the database is off: an agent that does not know
		// the call is too old, and the UI says so before anyone turns it on
		st, err := db.DatabaseStatus(ctx, v.ID)
		switch {
		case errors.Is(err, nodes.ErrAgentTooOld):
			out.Supported, out.AgentTooOld, out.Reason = false, true, dbErrMessage(err)
		case errors.Is(err, nodes.ErrOffline):
			out.Offline, out.StatusError = true, dbErrMessage(err)
		case errors.Is(err, serverdb.ErrNoDocker):
			out.Supported, out.Reason = false, dbErrMessage(err)
		case err != nil:
			out.StatusError = dbErrMessage(err)
		case out.Enabled || st.Exists:
			out.Status = &st
		}
	}
	if s.pma != nil {
		set, _ := phpmyadmin.LoadSettings(r.Context(), s.store)
		out.PhpMyAdmin.Enabled = set.Enabled
		switch {
		case !set.Enabled:
			out.PhpMyAdmin.Reason = "phpMyAdmin is off. An admin turns it on in Settings, Database."
		case !s.nodes.IsLocal(v.NodeID):
			out.PhpMyAdmin.Reason = "phpMyAdmin reaches databases on the panel's own node only."
		default:
			if _, err := s.pma.Ready(r.Context()); err != nil {
				out.PhpMyAdmin.Reason = err.Error()
			} else {
				out.PhpMyAdmin.Available = true
			}
		}
	} else {
		out.PhpMyAdmin.Reason = "phpMyAdmin needs the panel's local node."
	}
	writeJSON(w, http.StatusOK, out)
}

// randomAlnum returns n random letters and digits (database passwords: no
// characters that need quoting in a plugin's config file).
func randomAlnum(n int) string {
	const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, 0, n)
	var b [1]byte
	for len(out) < n {
		rand.Read(b[:])
		if int(b[0]) < 256-256%len(alnum) {
			out = append(out, alnum[int(b[0])%len(alnum)])
		}
	}
	return string(out)
}

// dbName is the database and user name of a server: s_ and its id's start.
func dbName(serverID string) string {
	id := strings.ToLower(serverID)
	var b strings.Builder
	for _, c := range id {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
		}
		if b.Len() == 12 {
			break
		}
	}
	return "s_" + b.String()
}

func (s *Server) putDatabase(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	var in struct {
		Enabled  bool  `json:"enabled"`
		MemoryMB *int  `json:"memory_mb"`
		Backup   *bool `json:"backup"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.MemoryMB != nil && (*in.MemoryMB < 256 || *in.MemoryMB > 16384) {
		problem(w, http.StatusBadRequest, "Give the database 256 MB to 16 GB of memory.")
		return
	}
	db, reason := s.dbRuntime(v)
	d, err := s.store.ServerDatabase(r.Context(), v.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internal(w, r, err)
		return
	}
	// a long first start (image pull, initialisation) must not end with the request
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), dbEnsureTimeout)
	defer cancel()
	uid := userFrom(r).ID

	if !in.Enabled {
		if d == nil {
			writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
			return
		}
		if d.Enabled && db != nil {
			if err := db.DatabaseStop(ctx, v.ID); err != nil {
				problem(w, http.StatusConflict, "The database could not be stopped: "+dbErrMessage(err))
				return
			}
		} else if d.Enabled {
			problem(w, http.StatusConflict, reason)
			return
		}
		d.Enabled = false
		if in.Backup != nil {
			d.Backup = *in.Backup
		}
		if err := s.store.SaveServerDatabase(r.Context(), d); err != nil {
			s.internal(w, r, err)
			return
		}
		if s.pma != nil {
			s.pma.EndSessions("", v.ID)
		}
		s.store.Audit(r.Context(), uid, "database.disabled", v.ID, v.Name)
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}

	if db == nil {
		problem(w, http.StatusConflict, reason)
		return
	}
	created := d == nil
	if created {
		port, err := s.freePort(r.Context(), v.NodeID, s.nodes.IsLocal(v.NodeID))
		if err != nil {
			problem(w, http.StatusConflict, err.Error())
			return
		}
		name := dbName(v.ID)
		d = &store.ServerDatabase{
			ServerID: v.ID, HostPort: port, Name: name, User: name,
			Password: randomAlnum(32), RootPassword: randomAlnum(40),
			Image: serverdb.DefaultImage, MemoryMB: defaultDBMemoryMB, Backup: true,
		}
	}
	if in.MemoryMB != nil {
		d.MemoryMB = *in.MemoryMB
	}
	if in.Backup != nil {
		d.Backup = *in.Backup
	}
	st, err := db.DatabaseEnsure(ctx, d.Spec())
	if err != nil {
		// keep the credentials: the data folder may hold them already
		d.Enabled = false
		if serr := s.store.SaveServerDatabase(r.Context(), d); serr != nil {
			s.internal(w, r, serr)
			return
		}
		s.log.Warn("database did not start", "server", v.ID, "err", err)
		problem(w, http.StatusConflict, "The database did not start: "+dbErrMessage(err))
		return
	}
	d.Enabled = true
	if st.Digest != "" {
		d.ImageDigest = st.Digest
	}
	if err := s.store.SaveServerDatabase(r.Context(), d); err != nil {
		s.internal(w, r, err)
		return
	}
	if created {
		s.store.Audit(r.Context(), uid, "database.created", v.ID, fmt.Sprintf("%s %s port %d", v.Name, d.Image, d.HostPort))
	} else {
		s.store.Audit(r.Context(), uid, "database.enabled", v.ID, fmt.Sprintf("%s memory=%d backup=%t", v.Name, d.MemoryMB, d.Backup))
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "status": st})
}

func (s *Server) deleteDatabaseData(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	var in struct {
		Confirm string `json:"confirm"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Confirm != v.Name {
		problem(w, http.StatusBadRequest, "Type the server's name to confirm.")
		return
	}
	if s.bk != nil && s.bk.Current(v.ID) != nil {
		problem(w, http.StatusConflict, "Wait for the running backup, restore or restart to finish.")
		return
	}
	d, err := s.store.ServerDatabase(r.Context(), v.ID)
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "This server has no database.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	db, reason := s.dbRuntime(v)
	if db == nil {
		problem(w, http.StatusConflict, reason)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	if err := db.DatabaseRemove(ctx, v.ID); err != nil {
		problem(w, http.StatusConflict, "The database could not be deleted: "+dbErrMessage(err))
		return
	}
	if err := s.store.DeleteServerDatabase(r.Context(), d.ServerID); err != nil {
		s.internal(w, r, err)
		return
	}
	if s.pma != nil {
		s.pma.EndSessions("", v.ID)
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "database.deleted", v.ID, v.Name)
	w.WriteHeader(http.StatusNoContent)
}

// removeServerDatabase deletes a deleted server's database on its node (best
// effort; the row goes with the server).
func (s *Server) removeServerDatabase(ctx context.Context, v *store.Server) {
	if _, err := s.store.ServerDatabase(ctx, v.ID); err != nil {
		return
	}
	if s.pma != nil {
		s.pma.EndSessions("", v.ID)
	}
	db, _ := s.dbRuntime(v)
	if db == nil {
		s.log.Warn("the deleted server's database could not be removed: no runtime", "server", v.ID)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if err := db.DatabaseRemove(ctx, v.ID); err != nil {
		s.log.Warn("the deleted server's database could not be removed", "server", v.ID, "err", err)
	}
}

// dbForRight loads the server and its enabled database for a user with the
// database right.
func (s *Server) dbForRight(w http.ResponseWriter, r *http.Request) (*store.Server, nodes.Databases) {
	v := s.loadServer(w, r)
	if v == nil {
		return nil, nil
	}
	if !s.can(r, v, store.RightDatabase) { // also checked by the route
		s.deny(w, r, v, store.RightDatabase)
		return nil, nil
	}
	d, err := s.store.ServerDatabase(r.Context(), v.ID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !d.Enabled) {
		problem(w, http.StatusConflict, "The server's database is off.")
		return nil, nil
	} else if err != nil {
		s.internal(w, r, err)
		return nil, nil
	}
	db, reason := s.dbRuntime(v)
	if db == nil {
		problem(w, http.StatusConflict, reason)
		return nil, nil
	}
	return v, db
}

func (s *Server) restartDatabase(w http.ResponseWriter, r *http.Request) {
	v, db := s.dbForRight(w, r)
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	st, err := db.DatabaseRestart(ctx, v.ID)
	if err != nil {
		problem(w, http.StatusConflict, "The database did not restart: "+dbErrMessage(err))
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "database.restarted", v.ID, v.Name)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) databaseLogs(w http.ResponseWriter, r *http.Request) {
	v, db := s.dbForRight(w, r)
	if db == nil {
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if n <= 0 {
		n = 200
	}
	text, err := db.DatabaseLogs(r.Context(), v.ID, min(n, 2000))
	if err != nil {
		problem(w, http.StatusConflict, dbErrMessage(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": text})
}

func (s *Server) openPhpMyAdmin(w http.ResponseWriter, r *http.Request) {
	v, db := s.dbForRight(w, r)
	if db == nil {
		return
	}
	if s.pma == nil {
		problem(w, http.StatusConflict, "phpMyAdmin needs the panel's local node.")
		return
	}
	if !s.nodes.IsLocal(v.NodeID) {
		problem(w, http.StatusConflict, "phpMyAdmin reaches databases on the panel's own node only.")
		return
	}
	base, err := s.pma.Ready(r.Context())
	if err != nil {
		problem(w, http.StatusConflict, err.Error())
		return
	}
	u := userFrom(r)
	tok, exp := s.pma.Token(u.ID, v.ID)
	s.store.Audit(r.Context(), u.ID, "database.phpmyadmin", v.ID, v.Name)
	writeJSON(w, http.StatusOK, map[string]any{"url": base + "/craterium/signon", "token": tok, "expires_at": exp.UTC()})
}

// PhpMyAdminLogin is the gate's Authorizer: the user must exist and still
// have the database right, the database must be on, on the local node.
func (s *Server) PhpMyAdminLogin(ctx context.Context, userID, serverID string) (phpmyadmin.Login, error) {
	u, err := s.store.UserByID(ctx, userID)
	if err != nil {
		return phpmyadmin.Login{}, errors.New("your account no longer exists")
	}
	v, err := s.store.Server(ctx, serverID)
	if err != nil {
		return phpmyadmin.Login{}, errors.New("the server no longer exists")
	}
	if !s.userCan(ctx, u, v, store.RightDatabase) {
		return phpmyadmin.Login{}, errors.New("you do not have the database right on this server")
	}
	if !s.nodes.IsLocal(v.NodeID) {
		return phpmyadmin.Login{}, errors.New("phpMyAdmin reaches databases on the panel's own node only")
	}
	d, err := s.store.ServerDatabase(ctx, serverID)
	if err != nil || !d.Enabled {
		return phpmyadmin.Login{}, errors.New("the server's database is off")
	}
	back := ""
	if e, err := s.settings(ctx); err == nil && e.PublicURL != "" {
		back = e.PublicURL + "/servers/" + v.ID
	}
	return phpmyadmin.Login{Host: serverdb.ContainerName(v.ID), Port: serverdb.Port, User: d.User, Password: d.Password, Database: d.Name, Back: back}, nil
}

// PanelURL is the panel's public URL ("" before onboarding saved one).
func (s *Server) PanelURL(ctx context.Context) string {
	if e, err := s.settings(ctx); err == nil {
		return e.PublicURL
	}
	return ""
}

type pmaSettingsView struct {
	phpmyadmin.Settings
	EffectivePort int               `json:"effective_port"`
	Status        phpmyadmin.Status `json:"status"`
}

func (s *Server) pmaView(ctx context.Context) (pmaSettingsView, error) {
	set, err := phpmyadmin.LoadSettings(ctx, s.store)
	if err != nil {
		return pmaSettingsView{}, err
	}
	return pmaSettingsView{Settings: set, EffectivePort: set.EffectivePort(s.cfg.Server.Addr), Status: s.pma.Status(ctx)}, nil
}

func (s *Server) getPhpMyAdmin(w http.ResponseWriter, r *http.Request) {
	if s.pma == nil {
		problem(w, http.StatusConflict, "phpMyAdmin needs the panel's local node.")
		return
	}
	out, err := s.pmaView(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) putPhpMyAdmin(w http.ResponseWriter, r *http.Request) {
	if s.pma == nil {
		problem(w, http.StatusConflict, "phpMyAdmin needs the panel's local node.")
		return
	}
	var in phpmyadmin.Settings
	if !decode(w, r, &in) {
		return
	}
	if err := in.Validate(s.cfg.Server.Addr); err != nil {
		problem(w, http.StatusBadRequest, err.Error()+".")
		return
	}
	if in.Enabled && s.proxyLn != nil && in.EffectivePort(s.cfg.Server.Addr) == s.proxyPort() {
		problem(w, http.StatusConflict, fmt.Sprintf("Port %d is the Minecraft proxy's port.", s.proxyPort()))
		return
	}
	if err := phpmyadmin.SaveSettings(r.Context(), s.store, in); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.phpmyadmin", "", fmt.Sprintf("enabled=%t port=%d url=%s", in.Enabled, in.Port, in.PublicURL))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	_ = s.pma.Reconcile(ctx) // the error shows in the status
	out, err := s.pmaView(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
